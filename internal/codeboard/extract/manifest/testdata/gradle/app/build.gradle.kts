plugins { application }

dependencies {
    implementation(project(":core"))
    implementation(projects.libs.net)
    implementation(libs.okio)
    implementation(libs.bundles.ktor)
    implementation(platform("com.squareup.okhttp3:okhttp-bom:4.12.0"))
    implementation("com.squareup.okhttp3:okhttp")
    implementation(kotlin("stdlib"))
    testImplementation("org.junit.jupiter:junit-jupiter:5.10.2")
    // implementation("com.example:commented:1.0")
}
