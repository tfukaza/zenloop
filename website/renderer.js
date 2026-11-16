import * as THREE from "./vendor/three.module.js";

export class GardenRenderer {
  constructor(canvas, sand) {
    this.canvas = canvas;
    this.sand = sand;
    this.quality = 1;
    this.renderer = new THREE.WebGLRenderer({
      canvas,
      antialias: true,
      alpha: false,
    });
    this.renderer.setClearColor(0xf5f5f5);
    this.renderer.shadowMap.enabled = true;
    this.renderer.shadowMap.type = THREE.PCFShadowMap;
    this.scene = new THREE.Scene();
    this.camera = new THREE.OrthographicCamera(-192, 192, 80, -80, 0.1, 600);
    this.camera.position.set(sand.width / 2, sand.height / 2, 400);
    this.camera.lookAt(sand.width / 2, sand.height / 2, 0);
    this.scene.add(new THREE.AmbientLight(0xffffff, 1.4));
    const light = new THREE.DirectionalLight(0xffffff, 2.2);
    light.position.set(90, 230, 180);
    light.target.position.set(sand.width / 2, sand.height / 2, 0);
    light.castShadow = true;
    light.shadow.mapSize.set(2048, 2048);
    Object.assign(light.shadow.camera, {
      left: -210,
      right: 210,
      top: 160,
      bottom: -160,
      near: 0.5,
      far: 450,
    });
    light.shadow.normalBias = 0.06;
    light.shadow.bias = -0.0001;
    light.shadow.radius = 2;
    this.scene.add(light, light.target);
    this.heights = new Float32Array(sand.bed.length);
    this.texture = new THREE.DataTexture(
      this.heights,
      sand.width,
      sand.height,
      THREE.RedFormat,
      THREE.FloatType,
    );
    this.texture.minFilter = this.texture.magFilter = THREE.NearestFilter;
    this.uniforms = {
      sandHeight: { value: this.texture },
      sandSize: { value: new THREE.Vector2(sand.width, sand.height) },
      sandTime: { value: 0 },
    };
    const groundMaterial = new THREE.MeshStandardMaterial({
      color: 0xffffff,
      roughness: 1,
    });
    groundMaterial.onBeforeCompile = (shader) => {
      Object.assign(shader.uniforms, this.uniforms);
      shader.vertexShader = `uniform sampler2D sandHeight;uniform vec2 sandSize;varying vec2 sandUV;\n${shader.vertexShader}`;
      shader.vertexShader = shader.vertexShader
        .replace(
          "#include <beginnormal_vertex>",
          `
        vec2 cell=1./sandSize;
        float left=texture2D(sandHeight,uv-vec2(cell.x,0)).r;
        float right=texture2D(sandHeight,uv+vec2(cell.x,0)).r;
        float bottom=texture2D(sandHeight,uv-vec2(0,cell.y)).r;
        float top=texture2D(sandHeight,uv+vec2(0,cell.y)).r;
        vec3 objectNormal=normalize(vec3((left-right)*.8,(bottom-top)*.8,1.));
      `,
        )
        .replace(
          "#include <begin_vertex>",
          `vec3 transformed=vec3(position.xy,texture2D(sandHeight,uv).r);sandUV=uv;`,
        );
      shader.fragmentShader = `uniform float sandTime;varying vec2 sandUV;
        float grainHash(vec2 p){return fract(sin(dot(p,vec2(127.1,311.7)))*43758.5453);}
        ${shader.fragmentShader}`;
      shader.fragmentShader = shader.fragmentShader.replace(
        "#include <shadowmap_pars_fragment>",
        "#include <shadowmap_pars_fragment>\n#include <shadowmask_pars_fragment>",
      );
      shader.fragmentShader = shader.fragmentShader.replace(
        "#include <opaque_fragment>",
        `
        vec2 grain=floor(sandUV*vec2(2400.,1600.));
        float noise=grainHash(grain);
        vec3 light=normalize(vec3(-.5,.7,1.4));
        float diffuse=dot(normal,light);
        vec3 micro=normalize(normal+vec3((noise-.5)*.65,(grainHash(grain+37.)-.5)*.65,0.));
        vec3 halfLight=normalize(light+vec3(.045*sin(sandTime*.55),.045*cos(sandTime*.47),1.));
        float pulse=pow(.5+.5*sin(sandTime*(2.5+grainHash(grain+19.)*3.)+grainHash(grain+71.)*6.283185),8.);
        float glint=pow(max(dot(micro,halfLight),0.),80.)*step(.90,noise)*.42+step(.94,noise)*pulse*.065;
        float shade=.96+(diffuse-.82)*.36+(noise-.5)*.035+glint;
        shade-=.22*(1.-getShadowMask());
        outgoingLight=pow(vec3(clamp(shade,0.,1.)),vec3(2.2));
        #include <opaque_fragment>
      `,
      );
    };
    const geometry = new THREE.PlaneGeometry(
      sand.width - 1,
      sand.height - 1,
      sand.width - 1,
      sand.height - 1,
    );
    const ground = new THREE.Mesh(geometry, groundMaterial);
    ground.position.set((sand.width - 1) / 2, (sand.height - 1) / 2, 0);
    ground.receiveShadow = true;
    this.scene.add(ground);
    this.resize();
  }
  resize() {
    const r = this.canvas.getBoundingClientRect(),
      aspect = r.width / r.height;
    // Keep the whole word visible on phones, without stretching the world.
    const width = Math.max(176, Math.min(this.sand.width - 2, 158 * aspect));
    const height = width / aspect;
    this.view = { width, height };
    Object.assign(this.camera, {
      left: -width / 2,
      right: width / 2,
      top: height / 2,
      bottom: -height / 2,
    });
    this.camera.updateProjectionMatrix();
    const dpr = Math.min(devicePixelRatio, 2) * this.quality;
    this.renderer.setPixelRatio(dpr);
    this.renderer.setSize(r.width, r.height, false);
  }
  point(clientX, clientY) {
    const r = this.canvas.getBoundingClientRect();
    return {
      x:
        this.sand.width / 2 +
        ((clientX - r.left) / r.width - 0.5) * this.view.width,
      y:
        this.sand.height / 2 +
        (0.5 - (clientY - r.top) / r.height) * this.view.height,
    };
  }
  render(time, reduced) {
    this.heights.set(this.sand.bed);
    this.texture.needsUpdate = true;
    this.uniforms.sandTime.value = reduced ? 0 : time;
    this.renderer.render(this.scene, this.camera);
  }
  reduceQuality() {
    if (this.quality <= 0.6) return;
    this.quality = Math.max(0.6, this.quality * 0.8);
    this.resize();
  }
}
